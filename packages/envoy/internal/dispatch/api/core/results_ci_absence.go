package core

import (
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
)

// StoredCIReader returns the reader that can use a capability check's database snapshot.
func (d Deps) StoredCIReader() (cievents.StoreReader, bool) {
	switch reader := d.CIEvidence.(type) {
	case nil:
		return cievents.StoreReader{}, true
	case cievents.StoreReader:
		return reader, true
	case *cievents.StoreReader:
		return *reader, true
	}
	return cievents.StoreReader{}, false
}
