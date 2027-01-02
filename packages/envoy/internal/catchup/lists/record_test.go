package lists

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
)

func TestAGapBeginsAtTheRecoveryOnlyIfThatNamesTheStoreBefore(t *testing.T) {
	t.Parallel()
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	lost := now.Add(-5 * time.Hour)
	c := &call{now: now.UnixMilli()}
	for _, row := range []struct {
		name     string
		before   string
		recovery stores.Recovery
		since    time.Time
		open     bool
	}{
		{"the store that the record names", "records-a", stores.Recovery{Before: "records-a", At: lost}, lost, false},
		{"another store", "records-0", stores.Recovery{Before: "records-a", At: lost}, now.Add(-72 * time.Hour), true},
		{"no recovery", "records-a", stores.Recovery{}, now.Add(-72 * time.Hour), true},
		{"neither names a store", "", stores.Recovery{}, now.Add(-72 * time.Hour), true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			since, open := c.recovered(row.before, row.recovery)
			require.Equal(t, row.since.UnixMilli(), since)
			require.Equal(t, row.open, open)
		})
	}
}
