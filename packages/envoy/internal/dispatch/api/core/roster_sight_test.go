package core

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestARosterKeepsItsReaderWhereTheContextNamesNone(t *testing.T) {
	t.Parallel()
	const agent, reader = "01a0e090-4848-7473-acc5-0000000000a1", "dan@example.com"
	read := buildRouteRoster([]envoy.Session{{SessionID: agent}})
	read.sight = &rosterSight{viewer: model.Viewer{Person: reader}}
	kept := read.readBy(t.Context())
	if !kept.hides(agent) || kept.sight.viewer.Person != reader {
		t.Errorf("a context that names no reader keeps the agent hidden: %t, want it hidden from %s", kept.hides(agent), reader)
	}
}
