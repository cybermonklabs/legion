package catchup_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup"
)

func TestWhenAReplicaHasAttendedForLongEnough(t *testing.T) {
	t.Parallel()
	const s, ms = time.Second, time.Millisecond
	bothClocks := time.Now()
	for clocks, zero := range map[string]time.Time{"both clocks": bothClocks, "the wall clock alone": bothClocks.Round(0)} {
		for name, row := range map[string]struct {
			events []catchup.Event
			at     time.Duration
			want   time.Duration
		}{
			"never there":                         {nil, 0, 41 * s},
			"just started":                        {[]catchup.Event{{0, catchup.Returns}}, 0, 41 * s},
			"started 40.999 seconds ago":          {[]catchup.Event{{0, catchup.Returns}}, 41*s - ms, ms},
			"started 41 seconds ago":              {[]catchup.Event{{0, catchup.Returns}}, 41 * s, 0},
			"away now":                            {[]catchup.Event{{0, catchup.Returns}, {99 * s, catchup.Leaves}}, 100 * s, 41 * s},
			"back after a millisecond":            {[]catchup.Event{{0, catchup.Returns}, {99 * s, catchup.Leaves}, {99*s + ms, catchup.Returns}}, 100 * s, 40*s + ms},
			"back for 40.999 seconds":             {[]catchup.Event{{0, catchup.Returns}, {60 * s, catchup.Leaves}, {61 * s, catchup.Returns}}, 102*s - ms, ms},
			"back for 41 seconds":                 {[]catchup.Event{{0, catchup.Returns}, {60 * s, catchup.Leaves}, {61 * s, catchup.Returns}}, 102 * s, 0},
			"confirmed again":                     {[]catchup.Event{{0, catchup.Returns}, {30 * s, catchup.Returns}}, 41 * s, 0},
			"stood still for 10 seconds":          {[]catchup.Event{{0, catchup.Returns}, {60 * s, catchup.StandsStill}}, 70 * s, 0},
			"stood still for 10.001 seconds":      {[]catchup.Event{{0, catchup.Returns}, {60 * s, catchup.StandsStill}}, 70*s + ms, 41 * s},
			"stood still for 5 minutes":           {[]catchup.Event{{0, catchup.Returns}, {60 * s, catchup.StandsStill}}, 360 * s, 41 * s},
			"stood still and lost its connection": {[]catchup.Event{{0, catchup.Returns}, {60 * s, catchup.StandsStill}, {121 * s, catchup.Leaves}, {121 * s, catchup.Returns}}, 131 * s, 31 * s},
		} {
			t.Run(name+" by "+clocks, func(t *testing.T) {
				t.Parallel()
				require.Equal(t, row.want, max(0, catchup.AttendedAfter(zero, row.events, row.at)))
			})
		}
	}
}

func TestAReplicaAttendsFromTheConfirmation(t *testing.T) {
	t.Parallel()
	asked := time.Now()
	confirmed := asked.Add(3 * time.Second)
	require.Equal(t, confirmed, catchup.AttendsFrom(asked, confirmed))
}

func TestAReplicaNotesItsClockWhileItWaitsForTheServer(t *testing.T) {
	t.Parallel()
	require.True(t, catchup.NotesWhileItAsks())
}
