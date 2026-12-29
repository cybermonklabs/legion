package barrierread

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestTheReadsMakeNoKubernetesWrite(t *testing.T) {
	for name, read := range both {
		t.Run(name, func(t *testing.T) {
			s := releaseStack(t)
			result, err := read(s)
			requirePassed(t, result, err)
			require.NotEmpty(t, s.cluster.calls)
			for _, call := range s.cluster.calls {
				require.True(t, strings.HasPrefix(call, "GET "), call)
				require.NotContains(t, call, "/deployments/")
				require.NotContains(t, call, "/replicasets/")
				require.Contains(t, call, "/namespaces/example-hub/")
			}
		})
	}
	t.Run("barrier-read-pod-refusal", func(t *testing.T) {
		s := releaseStack(t)
		set(s.object("pod", "example-nats-1"), olderRev, "metadata", "labels", revisionLabel)
		result, err := s.read()
		requireRefused(t, result, err, Refusal{Rule: RuleHubPodOfOtherRevision, Pods: []string{"example-nats-1"}, Object: olderRev, Remedy: RemedyRestartHubPods})
		for _, call := range s.cluster.calls {
			require.True(t, strings.HasPrefix(call, "GET "), call)
		}
	})
	t.Run("step-read-refusal", func(t *testing.T) {
		s := releaseStack(t)
		s.rel.compares[floor+"..."+renderCommit] = Behind
		result, err := s.stepRead()
		requireRefused(t, result, err, Refusal{Rule: RuleRenderReleaseBeforeFloor, Object: renderTag, Commits: []string{renderCommit}, Compared: Behind})
		require.NotEmpty(t, s.cluster.calls)
		for _, call := range s.cluster.calls {
			require.True(t, strings.HasPrefix(call, "GET "), call)
		}
	})
}
