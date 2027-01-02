package wirekit

import (
	"github.com/cybermonklabs/legion/dispatch/internal/platform/refusalform"
)

type ApiVersion int

const (
	ApiV1 ApiVersion = 1
	ApiV2 ApiVersion = 2
)

type MountKey struct{}

func (version ApiVersion) RefusalForm() refusalform.Form {
	if version == ApiV2 {
		return refusalform.V2
	}
	return refusalform.V1
}
