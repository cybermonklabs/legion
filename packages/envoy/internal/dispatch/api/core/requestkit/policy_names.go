package requestkit

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

type (

	//go:fix inline
	readWrites = core.ReadWrites

	//go:fix inline
	BodyKind = core.BodyKind

	//go:fix inline
	requestPart = core.RequestPart

	//go:fix inline
	routeIndexPosition = core.RouteIndexPosition
)

const (

	//go:fix inline
	AsOfUnset = core.AsOfUnset

	//go:fix inline
	includedPageMax = core.IncludedPageMax

	//go:fix inline
	BodyNone = core.BodyNone

	//go:fix inline
	ProjectPathMarkedDocument = core.ProjectPathMarkedDocument

	//go:fix inline
	SightUnset = core.SightUnset

	//go:fix inline
	documentOwnerNone = core.DocumentOwnerNone
)
