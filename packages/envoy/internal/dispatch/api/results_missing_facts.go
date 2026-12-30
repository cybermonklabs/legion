package api

import "github.com/sjawhar/envoy/internal/dispatch/api/core"

type ResultsFacts = core.ResultsFacts

func NewResultsFacts(deps core.Deps) *ResultsFacts {
	return core.NewResultsFacts(deps)
}
