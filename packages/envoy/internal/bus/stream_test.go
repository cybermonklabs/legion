package bus_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
)

// The notification stream carries exactly the subjects main's stream.go wrote, in its order: the
// list below is written from that text and not read from the code, so a name added beside the
// stream's subjects, a barrier or a prefix, cannot narrow or widen what the stream captures. A kept
// copy, a resume record and a takeover record stay captured whole, notifications.envoy.kept.>
// among them.
func TestStreamCarriedSubjectsAreMainsList(t *testing.T) {
	t.Parallel()
	require.Equal(t, []string{
		"notifications.agent.>",
		"notifications.dispatch.>",
		"notifications.github.>",
		"notifications.slack.>",
		"notifications.legion.>",
		"notifications.ghostwispr.>",
		"notifications.whatsapp.>",
		"notifications.team.>",
		"notifications.envoy.exceptions.notifications.agent.>",
		"notifications.envoy.exceptions.notifications.team.>",
		"notifications.envoy.kept.>",
		"notifications.envoy.resume.>",
		"notifications.envoy.takeover.>",
	}, bus.StreamCarriedSubjects())
}
