package daemon

import (
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The scheduling proof finds each ask's publication by its key (namesAskRow), so a key form the
// daemon writes and the matcher does not read makes the proof count every ask as unpublished. The
// keys of this release are built with the record package's own functions, so a change of their form
// fails here rather than in a four-hour kind run; the control trees' forms are written out, since
// their daemons write them still. A key of another row, of a row's id with another created_at, or of
// another claim names none of the claim's asks, whichever field of it reads as the row's id.
func TestTheSchedulingProofFindsAnAskPublicationByItsRowAndItsCreatedAt(t *testing.T) {
	t.Parallel()
	const own, other = claim.Token("legion-csched-sched-1-tester"), claim.Token("legion-csched-sched-1-implementer")
	created := time.Date(2026, 12, 21, 14, 30, 0, 123456000, time.UTC)
	micros := strconv.FormatInt(created.UnixMicro(), 10)
	rows := map[string]string{"71": micros}
	for _, tc := range []struct {
		key  string
		want bool
	}{
		{record.UpdateAskKey(own, 71, created), true},
		{"envoy.role.forward." + record.UpdateAskKey(own, 71, created), true},
		{record.OutboxPublishKey(71, created), true},
		{"legion-update-ask:" + string(own) + ":71", true},
		{record.OutboxKey(71), true},
		{record.UpdateAskKey(own, 72, created), false},
		{record.OutboxPublishKey(72, created), false},
		{"legion-outbox:72:71", false},
		{record.UpdateAskKey(own, 71, created.Add(time.Microsecond)), false},
		{record.OutboxPublishKey(71, created.Add(-time.Microsecond)), false},
		{record.UpdateAskKey(other, 71, created), false},
		{"legion-update-ask:" + string(own) + ":7", false},
		{"legion-update-ask:" + string(own) + ":71:", false},
		{micros, false},
	} {
		if got := namesAskRow(tc.key, string(own), rows); got != tc.want {
			t.Errorf("namesAskRow(%q) = %t, want %t", tc.key, got, tc.want)
		}
	}
}
