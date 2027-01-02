//go:build natslive

package catchup_test

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestAListThatComesWhileFanoutIsAwayStopsNothing stores a list and mail through the read service while fan-out is stopped.
func TestAListThatComesWhileFanoutIsAwayStopsNothing(t *testing.T) {
	const session = "ses_a"
	h := startFullHub(t, session)
	h.fanout.stops()
	h.follows(session)
	h.sends(session)
	h.fanout = h.startsFanout("")
	h.passesAll()
	require.Equal(t, h.sent[session], logNumbers(h.hears(session).copies[session]))
}
