package bus

import (
	"strconv"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"
)

// The private-projects list's completion marker counts only in the one form Dispatch writes,
// time.Now().UTC().Format(time.RFC3339Nano): the same time at +02:00 or at +00:00, a fraction that ends
// in a zero, and a value that holds no time do not count, and neither does Dispatch's own value where
// the NATS server wrote the entry.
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
			found, counts := PrivateProjectsMarker(Held{Entries: []nats.KeyValueEntry{
				leaderEntry{bucket: PrivateProjectsBucket, key: PrivateProjectsSyncedKey, value: []byte(row.value), servers: row.server},
			}})
			require.True(t, found, "the marker was not found")
			require.Equal(t, row.counts, counts, "whether %q counts", row.value)
		})
	}
	found, counts := PrivateProjectsMarker(Held{Entries: []nats.KeyValueEntry{leaderEntry{bucket: PrivateProjectsBucket, key: "PRIV", value: []byte(dispatchs)}}})
	require.False(t, found, "a project's key was read as the marker")
	require.False(t, counts)
}

func TestASwitchToPrivateIsDatedByTheKeyOrElseByWhenNATSStoredIt(t *testing.T) {
	t.Parallel()
	stored := time.Date(2026, 12, 31, 14, 5, 9, 123456780, time.UTC)
	switched := stored.Add(-time.Hour).Truncate(time.Microsecond)
	micros := strconv.FormatInt(switched.UnixMicro(), 10)
	for _, row := range []struct {
		name   string
		value  string
		server bool
		want   time.Time
	}{
		{"a switch that is done", micros + " committed", false, switched},
		{"a switch that is under way", micros + " preparing", false, switched},
		{"a cancelled switch", micros + " cancelled", false, stored},
		{"a revision without a state", micros, false, stored},
		{"a value of no switch", "private", false, stored},
		{"revision 0", "0 committed", false, stored},
		{"a negative revision", "-5 committed", false, stored},
		{"a revision that is no number", "soon committed", false, stored},
		{"a JSON object", `{"revision":1}`, false, stored},
		{"no value", "", false, stored},
		{"a switch in an entry that the server wrote", micros + " committed", true, stored},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			at := SwitchedToPrivateAt(leaderEntry{bucket: PrivateProjectsBucket, key: "PRIV", value: []byte(row.value), created: stored, op: nats.KeyValuePut, servers: row.server})
			require.WithinDuration(t, row.want, at, time.Microsecond)
		})
	}
}
