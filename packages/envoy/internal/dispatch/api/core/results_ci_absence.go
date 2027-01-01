package core

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cievents"
)

func (d Deps) StoredCIEvidence() bool {
	switch d.CIEvidence.(type) {
	case nil, cievents.StoreReader, *cievents.StoreReader:
		return true
	}
	return false
}
