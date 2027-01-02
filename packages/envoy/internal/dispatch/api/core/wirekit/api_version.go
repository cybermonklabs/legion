package wirekit

import (
	"github.com/sjawhar/envoy/internal/dispatch/platform/refusalform"
)

type ApiVersion int

const (
	ApiV1 ApiVersion = 1
	ApiV2 ApiVersion = 2
)

type MountKey struct{}

// RouteMount is what a context carries under MountKey. ServedRoute is false where the mount serves no route, as in the
// server's own work.
type RouteMount interface {
	ServedRoute() (name string, served bool)
}

func (version ApiVersion) RefusalForm() refusalform.Form {
	if version == ApiV2 {
		return refusalform.V2
	}
	return refusalform.V1
}
