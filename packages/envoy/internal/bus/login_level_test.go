package bus_test

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natsgrant"
)

// TestLoginLevelRecordListenerCapture holds the protected families that ENVOY_NOTIFICATIONS captures
// to a list. A login service below the level of a family's deny still lets others publish on it.
func TestLoginLevelRecordListenerCapture(t *testing.T) {
	t.Parallel()
	var captured []string
	for _, family := range natsgrant.ProtectedFamilies() {
		if slices.ContainsFunc(bus.StreamCarriedSubjects(), func(carried string) bool { return natsgrant.SubjectsOverlap(carried, family.Capture) }) {
			captured = append(captured, family.Capture)
		}
	}
	require.Equal(t, []string{
		"notifications.envoy.kept.session.>", "notifications.envoy.kept.daemon.>", "notifications.envoy.kept.cutoff.>", "notifications.envoy.kept.fence.>",
		"notifications.envoy.kept.role.>", "notifications.envoy.kept.expired.>", "notifications.envoy.kept.for.>",
		"notifications.envoy.kept.for.*.role.>", "notifications.envoy.kept.cursor.>", "notifications.envoy.kept.for.*.cursor.>", "notifications.envoy.kept.unseen", "notifications.envoy.resume.>", "notifications.envoy.takeover.>",
		"notifications.envoy.exceptions.notifications.agent.>", "notifications.envoy.exceptions.notifications.team.>",
		"notifications.envoy.kept.delivery-permit.>", "notifications.envoy.kept.delivery-duplicate.>",
		"notifications.legion.wake", "notifications.legion.*.wake",
		"private.*.notifications.legion.wake",
		"notifications.legion.*.input.v1.>", "notifications.envoy.github_rate.>",
	}, captured,
		"the stream captures a protected family for the first time: before a release that does, the hub of each stack needs the login level that natslevel.FirstDeny gives the family's deny; then add the family here")
}
