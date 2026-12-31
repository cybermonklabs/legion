package bus_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
)

// The notification stream carries exactly these subjects, in this order: the list is written by
// hand, not read from the code, so a name added beside the stream's subjects, a barrier or a
// prefix, cannot narrow or widen what the stream captures. A kept copy, a resume record and a
// takeover record stay captured whole, notifications.envoy.kept.> among them.
func TestStreamCarriedSubjectsAreMainsList(t *testing.T) {
	t.Parallel()
	require.Equal(t, []string{
		"notifications.agent.>",
		"notifications.dispatch.>",
		"private.*.notifications.dispatch.issue.>",
		"private.*.notifications.dispatch.project.>",
		"private.*.notifications.dispatch.document.>",
		"private.*.notifications.dispatch.record.>",
		"private.*.notifications.legion.wake",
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
		"envoy.private.direct_send.>",
		"notifications.envoy.github_rate.>",
	}, bus.StreamCarriedSubjects())
}
