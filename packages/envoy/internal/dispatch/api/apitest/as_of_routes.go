//go:build testhooks

package apitest

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
)

const ExclusionRosterService = "roster-reader"

type CutRecorder struct {
	Runs []string
}

func (c *CutRecorder) Handler(w http.ResponseWriter, r *http.Request) {
	cut, carried := asof.CutFrom(r.Context())
	seen := ""
	if carried {
		seen = cut.String()
	}
	c.Runs = append(c.Runs, seen)
	w.WriteHeader(http.StatusNoContent)
}
