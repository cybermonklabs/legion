package graphkit

// written (writeNodeState, refuseDeletedStandingDocument), as the pointer route's write out of

import (
	"slices"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"

	"github.com/cybermonklabs/legion/dispatch/internal/refs"
)

func NodeGone(kind, address string) error {
	if slices.Contains(refs.StandingKinds(), kind) {
		return core.Errorf(apicode.NodeGone, "the %s %s is gone, and gone is final: no write writes on it", kind, address)
	}
	return core.Errorf(apicode.NodeGone, "the %s %s is gone: no write writes on it", kind, address)
}
