package sandbox

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/runtimetest"
)

func TestRuntimeSuite(t *testing.T) {
	t.Parallel()
	runtimetest.Run(t, func(t *testing.T, _ runtime.Backend) runtimetest.Fixture {
		g := newRig(t, nil)
		return runtimetest.Fixture{
			Runtime:   g.r,
			StopGrace: g.r.terminationGrace,
			Spec: func(role claim.Role, generation uint64) runtime.SpawnSpec {
				token, err := claim.NewToken(testProject, testTree, role)
				if err != nil {
					t.Fatal(err)
				}
				g.launcher(token)
				return nextGeneration(testSpec(t, token, role, testTree), generation)
			},
		}
	})
}
