//go:build testhooks

package callerfixture

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/internal/contracts"
)

var _ = callerRequestRows.Add("callerRequestRows", map[string]CallerRequest{
	http.MethodGet + " " + core.LiveSocketPatternForTest: func(_ *testing.T, w *CallerWorld, m CallerMount) func(t *testing.T) CallerBuilt {
		return w.ReadsBuild(m, func(*testing.T) CallerSend {
			return CallerSend{Method: http.MethodGet, Target: core.LiveSocketPatternForTest + "?" + contracts.LiveSocketWebBuildParam + "=dev"}
		})
	},
})
