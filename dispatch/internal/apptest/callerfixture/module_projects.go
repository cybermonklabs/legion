//go:build testhooks

package callerfixture

import (
	"net/http"
	"testing"

	apiaccess "github.com/cybermonklabs/legion/dispatch/internal/api/access"
)

var _ = callerRequestChanges.Add("callerRequestChanges", map[string]func(CallerRequest) CallerRequest{
	http.MethodPut + " /api/v2" + apiaccess.ProjectPrivacyAckPatternForTest: callerPrivacyReopened,
})

func callerPrivacyReopened(build CallerRequest) CallerRequest {
	return func(t *testing.T, w *CallerWorld, m CallerMount) func(t *testing.T) CallerBuilt {
		made := build(t, w, m)
		return func(t *testing.T) CallerBuilt {
			built := made(t)
			w.reopenPrivacyPreparation(t, built.Target.Project)
			return built
		}
	}
}
