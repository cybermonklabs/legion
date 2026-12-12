//go:build envoyharnessrefusal

package main

// The load harness's edge_release_failed fault (fault_refusal.go): a registration that names
// edge_release_failed meets a release of the session's claims of other projects' roles that the
// store answered with a refusal, as it answers a claim record no read decodes, which the harness
// stores with no request of the listener.

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/bus"
)

func init() {
	faultRefusalEdgeRelease = func(r *http.Request) error {
		if !faultRefusalNamed(r, refusedEdgeReleaseFailed) {
			return nil
		}
		return fmt.Errorf("the load harness's fault build refused the release of a role claim: %w", bus.ErrRefused)
	}
}
