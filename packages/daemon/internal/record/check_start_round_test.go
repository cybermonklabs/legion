package record

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

func TestOnlyAProductionCheckStartKeepsItsPodRound(t *testing.T) {
	t.Parallel()
	const start = `"op":"start","tree":"LEGION-3","role":"tester","generation":2,"checkLook":4,"lookId":"current-look","checkOpenedAt":"2026-12-27T00:00:00Z"`
	cases := []struct {
		name, payload string
		want          string
		invalid       bool
	}{
		{name: "ordinary look", payload: start},
		{name: "waiting without a mark", payload: start + `,"roundFence":{"treeGeneration":7}`, want: `{"treeGeneration":7}`},
		{name: "the same start owns its mark", payload: start + `,"roundFence":{"treeGeneration":7,"podUid":"old-pod","operation":"original-start"}`,
			want: `{"treeGeneration":7,"podUid":"old-pod","operation":"original-start"}`},
		{name: "no operation for a UID", payload: start + `,"roundFence":{"treeGeneration":7,"podUid":"old-pod"}`, invalid: true},
		{name: "no UID for an operation", payload: start + `,"roundFence":{"treeGeneration":7,"operation":"original-start"}`, invalid: true},
		{name: "missing tree generation", payload: start + `,"roundFence":{}`, invalid: true},
		{name: "not a production check", payload: `"op":"start","tree":"LEGION-3","role":"tester","generation":2,"roundFence":{"treeGeneration":7}`, invalid: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			row := OutboxRow{ID: 401, Issue: "LEGION-3", Kind: OutboxKindSupervise, Payload: []byte("{" + tc.payload + "}")}
			decoded, err := DecodeOutboxPayload(row)
			if tc.invalid {
				if err == nil {
					t.Fatal("the queue accepted a fence without its production-start identity")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			check := decoded.(SuperviseRequest)
			if check.Role != claim.RoleTester || check.LookID != "current-look" || check.CheckLook != 4 {
				t.Fatalf("the queue changed the original look: %+v", check)
			}
			saved, err := json.Marshal(check)
			if err != nil {
				t.Fatal(err)
			}
			var keys map[string]json.RawMessage
			if err := json.Unmarshal(saved, &keys); err != nil {
				t.Fatal(err)
			}
			if got := string(keys["roundFence"]); got != tc.want {
				t.Fatalf("the queue rewrote its fence to %q; want %q", got, tc.want)
			}
		})
	}
}
