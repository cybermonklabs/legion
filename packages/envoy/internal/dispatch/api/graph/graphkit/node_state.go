package graphkit

// written (writeNodeState, refuseDeletedStandingDocument), as the pointer route's write out of

import (
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
)

func NodeGone(kind, address string) error {
	if slices.Contains(refs.StandingKinds(), kind) {
		return core.Errorf(apicode.NodeGone, "the %s %s is gone, and gone is final: no write writes on it", kind, address)
	}
	return core.Errorf(apicode.NodeGone, "the %s %s is gone: no write writes on it", kind, address)
}
