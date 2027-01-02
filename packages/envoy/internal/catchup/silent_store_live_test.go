//go:build natslive

package catchup_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
)

func TestMailComesThoughAQuestionForItGotLost(t *testing.T) {
	const session, copies = "ses_a", 3
	h := startMailHub(t, session)
	relay := testnats.StartUnansweredRelayOn(t, h.store.URLs()[0], valueRead+fanoutStream)
	r := h.run(runsAs{url: relay.URL()})
	s := h.session(session)
	s.signIn(ownTopic)
	h.fanoutReads(session)
	h.fills(session, copies)
	relay.Arm(1)
	page, answered := s.program(r).asksOnce(0)
	require.True(t, answered)
	require.Len(t, page.Copies, copies)
}
