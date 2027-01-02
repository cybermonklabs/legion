package bus_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
)

// The notification stream carries exactly these subjects, in this order: the list is written by
// hand, not read from the code, so a name added beside the stream's subjects, a barrier or a
// prefix, cannot narrow or widen what the stream captures. A kept copy, a resume record, a
// takeover record and a holder marker stay captured whole, notifications.envoy.kept.> among them.
func TestStreamCarriedSubjectsAreMainsList(t *testing.T) {
	t.Parallel()
	require.Equal(t, 12, bus.StreamConfigGeneration, "the generation of the list below: a change of the list takes the next one")
	require.Equal(t, []string{
		"notifications.agent.>",
		"notifications.dispatch.>",
		"notifications.github.>",
		"notifications.slack.>",
		"notifications.legion.>",
		"private.*.notifications.legion.wake",
		"notifications.ghostwispr.>",
		"notifications.whatsapp.>",
		"notifications.team.>",
		"notifications.envoy.exceptions.notifications.agent.>",
		"notifications.envoy.exceptions.notifications.team.>",
		"notifications.envoy.kept.>",
		"notifications.envoy.resume.>",
		"notifications.envoy.takeover.>",
		"envoy.private.direct_send.>",
		"notifications.envoy.holder.>",
		"notifications.envoy.github_rate.>",
	}, bus.StreamCarriedSubjects())
}
