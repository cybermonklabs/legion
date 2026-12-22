package supervise

import (
	"strings"
	"testing"
)

// A fresh session after an abandoned one is told to read the branch its task works on: the
// delivery's branch, else the issue's own.
func TestTheAbandonedSessionsSentenceNamesTheDeliverysBranch(t *testing.T) {
	t.Parallel()
	c := Claim{Token: testToken, Issue: "LEGION-208", Role: "implementer", Abandoned: AbandonedSession{Session: "ses-1", Why: "too large"}}
	for _, tc := range []struct {
		d    *Delivery
		want string
	}{
		{&Delivery{Branch: "legion/LEGION-208.b"}, "your branch legion/LEGION-208.b "},
		{&Delivery{}, "your branch legion/LEGION-208 "},
		{nil, "your branch legion/LEGION-208 "},
	} {
		if got := abandonedTask(c, tc.d, true); !strings.Contains(got, tc.want) {
			t.Fatalf("the abandoned session's sentence for %#v = %q, want it to name %q", tc.d, got, tc.want)
		}
	}
}
