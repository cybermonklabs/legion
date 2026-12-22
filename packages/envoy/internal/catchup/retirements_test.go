//go:build natslive

package catchup_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/listenerwire"
)

// An owner retirement's change id is the first 16 bytes of SHA-256 over
// "envoy.catchup.owner-retirement.v1", a zero byte, sid and ctx each after its u32 big-endian byte
// length, then term and revision as u64 big-endian, in lowercase hex. It comes from the decoded
// values, so a body with other whitespace or member order names the same retirement on every
// replica, and another term or revision names another. Each want was computed apart from this
// package, by Python's hashlib over that byte sequence.
func TestAnOwnerRetirementsChangeIDHashesItsDecodedValues(t *testing.T) {
	t.Parallel()
	const ctx = "1661db37852b3bb0837e5b3abec5f483bc87aa19ea6bfd259f3a66d12a432b73"
	for _, row := range []struct {
		name, body, want string
	}{
		{"the canonical body", `{"v":2,"sid":"ses_a","ctx":"` + ctx + `","term":7,"revision":120}`, "d9447d0b23cf4eead990ea41671e3bbc"},
		{"whitespace and another member order", "{ \"revision\": 120,\n  \"term\": 7, \"ctx\": \"" + ctx + "\", \"sid\": \"ses_a\", \"v\": 2 }", "d9447d0b23cf4eead990ea41671e3bbc"},
		{"another term", `{"v":2,"sid":"ses_a","ctx":"` + ctx + `","term":8,"revision":120}`, "7a947a2f8e92cd26539f8e40db16fa81"},
		{"another revision", `{"v":2,"sid":"ses_a","ctx":"` + ctx + `","term":7,"revision":121}`, "26736f3aa4c15a29c9dbd6031497d638"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			request, err := listenerwire.DecodeCatchup[listenerwire.CatchupOwnerRetirementRequest]([]byte(row.body))
			if err != nil {
				t.Fatalf("decode %s: %v", row.body, err)
			}
			if got := catchup.OwnerRetirementChange(request); got != row.want {
				t.Errorf("the change id of %s is %s, want %s", row.body, got, row.want)
			}
		})
	}
}
