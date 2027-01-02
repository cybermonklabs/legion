package graphkit

// written (writeNodeState, refuseDeletedStandingDocument), as the pointer route's write out of

import (
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func NodeGone(kind, address string) error {
	named := graphstore.StoredLinkKind(kind)
	if slices.Contains(refs.StandingKinds(), kind) {
		return core.Errorf(apicode.NodeGone, "the %s %s is gone, and gone is final: no write writes on it", named, address)
	}
	return core.Errorf(apicode.NodeGone, "the %s %s is gone: no write writes on it", named, address)
}
