package api

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

type (

	//go:fix inline
	readWrites = core.ReadWrites

	//go:fix inline
	bodyKind = core.BodyKind

	//go:fix inline
	requestPart = core.RequestPart

	//go:fix inline
	routeIndexPosition = core.RouteIndexPosition
)

const (

	//go:fix inline
	asOfUnset = core.AsOfUnset

	//go:fix inline
	includedPageMax = core.IncludedPageMax

	//go:fix inline
	bodyNone = core.BodyNone

	//go:fix inline
	projectPathMarkedDocument = core.ProjectPathMarkedDocument

	//go:fix inline
	sightUnset = core.SightUnset

	//go:fix inline
	documentOwnerNone = core.DocumentOwnerNone
)
