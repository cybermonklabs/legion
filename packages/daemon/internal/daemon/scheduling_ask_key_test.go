package daemon

import (
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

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
