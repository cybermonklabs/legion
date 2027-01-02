package bus

import (
	"maps"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/contracts"
)

func rootsWithoutAMark(roots []string) []string {
	return slices.DeleteFunc(slices.Clone(roots), func(root string) bool {
		_, marked := streamRootReach[root]
		return marked
	})
}

func TestEveryRootOfTheStreamSaysWhetherAProgramReadsItWithItsOwnConsumer(t *testing.T) {
	t.Parallel()
	roots := StreamCapturableSubjects()
	require.Empty(t, rootsWithoutAMark(roots), "mark each new root in streamRootReach")
	declared := slices.Concat(streamSubjects, listenerOwnStreamLanes, readerOwnStreamLanes, streamFilterLanes)
	require.ElementsMatch(t, declared, slices.Collect(maps.Keys(streamRootReach)), "a mark names no root of the stream")
	require.Equal(t, []string{"notifications.unmarked.>"}, rootsWithoutAMark(append(roots, "notifications.unmarked.>")), "control: a root without a mark")
}

func TestOnlyTheTeamsOfficeAndWhatsAppTopicsAreOpenToPrograms(t *testing.T) {
	t.Parallel()
	var open []string
	for root, reach := range streamRootReach {
		require.Contains(t, []programReach{rootOpen, rootProtected}, reach, root)
		if reach == rootOpen {
			open = append(open, root)
			require.False(t, OverlapsPrivateStreamSubject(root), "%s holds mail or another private subject", root)
		}
	}
	require.ElementsMatch(t, []string{"notifications.team.>", "notifications.ghostwispr.>", "notifications.whatsapp.>"}, open)
	require.True(t, OverlapsPrivateStreamSubject(contracts.AgentTopicPrefix+">"), "control: an agent's mail is private")
}

func TestAProgramsOwnConsumerStaysInOneOpenRoot(t *testing.T) {
	t.Parallel()
	for _, topic := range []string{
		"notifications.team.>",
		"notifications.team.deploys",
		"notifications.team.program.billing.>",
		"notifications.ghostwispr.room",
		"notifications.whatsapp.>",
	} {
		require.True(t, OpenToPrograms(topic), topic)
	}
	for _, topic := range []string{
		"notifications.team",
		"notifications.teams.deploys",
		"notifications.Team.deploys",
		"notifications.>",
		"notifications.*.deploys",
		">",
		"notifications.agent.ses_a",
		"notifications.github.example.example.>",
		"notifications.dispatch.issue.>",
		"notifications.unmarked.x",
		"private.PRIV.notifications.team.deploys",
		ExceptionTopicPrefix + "notifications.team.deploys",
	} {
		require.False(t, OpenToPrograms(topic), topic)
	}
}
