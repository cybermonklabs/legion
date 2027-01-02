package bus

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// The private-projects list's completion marker counts only in the one form Dispatch writes,
// time.Now().UTC().Format(time.RFC3339Nano), and not where the NATS server wrote the entry.
func TestThePrivateProjectsMarkerCountsOnlyTheFormDispatchWrites(t *testing.T) {
	t.Parallel()
	dispatchs := time.Date(2026, 12, 31, 14, 5, 9, 123456780, time.UTC).Format(time.RFC3339Nano)
	require.Equal(t, "2026-12-31T14:05:09.12345678Z", dispatchs)
	for _, row := range []struct {
		name   string
		value  string
		server bool
		counts bool
	}{
		{"Dispatch's own value", dispatchs, false, true},
		{"Dispatch's value at a whole second", "2026-12-21T00:00:00Z", false, true},
		{"the same time at +02:00", "2026-12-31T16:05:09.12345678+02:00", false, false},
		{"the same time at +00:00", "2026-12-31T14:05:09.12345678+00:00", false, false},
		{"a fraction that ends in a zero", "2026-12-31T14:05:09.123456780Z", false, false},
		{"a whole second with a fraction of zeros", "2026-12-21T00:00:00.000Z", false, false},
		{"no time", "by hand", false, false},
		{"Dispatch's own value that the server wrote", dispatchs, true, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, row.counts, PrivateProjectsMarkerCounts(row.value, row.server), "whether %q counts", row.value)
		})
	}
}
