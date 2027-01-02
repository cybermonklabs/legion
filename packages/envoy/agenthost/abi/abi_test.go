package abi_test

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/envoy/agenthost/abi"
	"github.com/sjawhar/envoy/agentsocket"
)

func TestTerminalReplyAddress(t *testing.T) {
	for _, tc := range []struct {
		name       string
		member     string
		wantSource string
	}{
		{name: "absent", wantSource: "owner"},
		{name: "null", member: `,"reply_address":null`},
		{name: "alias", member: `,"reply_address":"child"`, wantSource: "child"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var view abi.SessionView
			wire := `{"session":"owner","title":"","machine_id":"","dir":"","connected":false,"topics":[],"refused":[]` + tc.member + `}`
			if err := json.Unmarshal([]byte(wire), &view); err != nil {
				t.Fatal(err)
			}
			got, err := json.Marshal(view)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != wire {
				t.Fatalf("GET /session = %s, want %s", got, wire)
			}
			var client agentsocket.Session
			if err := json.Unmarshal(got, &client); err != nil {
				t.Fatal(err)
			}
			if got := client.DirectSource(); got != tc.wantSource {
				t.Fatalf("client source = %q, want %q", got, tc.wantSource)
			}
		})
	}
	var view abi.SessionView
	if err := json.Unmarshal([]byte(`{"reply_address":42}`), &view); err == nil {
		t.Fatal("accepted a numeric reply_address")
	}
}
