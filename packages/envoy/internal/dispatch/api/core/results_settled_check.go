package core

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func StampChecks(markdown string, offsets []pmdoc.BlockOffset, checks []displaymodel.CheckBlock, version int) error {
	byID := make(map[string]*displaymodel.CheckBlock, len(checks))
	for i := range checks {
		byID[checks[i].BlockID] = &checks[i]
	}
	for _, offset := range offsets {
		if check := byID[offset.ID]; offset.Type == "check" && check != nil {
			check.Version, check.SHA256 = version, refs.BlockTextSum(markdown[offset.From:offset.To])
			delete(byID, offset.ID)
			if len(byID) == 0 {
				return nil
			}
		}
	}
	return fmt.Errorf("no rendered text for %d check blocks", len(byID))
}
