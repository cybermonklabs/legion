package going

import (
	"errors"

	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

var errNoRunGrant = errors.New("api: a command-bar route was reached with no grant its caller rule built")

func grantedRun(r *http.Request) (core.GoingGrant, error) {
	grant, ok := r.Context().Value(core.RunGrantKey{}).(core.GoingGrant)
	if !ok {
		return core.GoingGrant{}, errNoRunGrant
	}
	return grant, nil
}
