package documents

import (
	"net/http"

	"golang.org/x/sync/semaphore"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apiroute"
)

type SourceMapsDeps struct {
	DashboardAssets      DashboardAssets
	Clock                func() clock.Clock
	RequireAuthenticated apiroute.RequireAuthenticated
	WriteHandlerError    apiroute.WriteHandlerError
	WriteError           func(http.ResponseWriter, *http.Request, apicode.Code, string)
	WriteRetryAfter      func(http.ResponseWriter, *http.Request, apicode.Code, int, string)
	AnswerNotModified    func(http.ResponseWriter, *http.Request, string) bool
}

type SourceMaps struct {
	deps           SourceMapsDeps
	sourceMapReads *semaphore.Weighted
}

func NewSourceMaps(deps SourceMapsDeps) SourceMaps {
	return SourceMaps{deps: deps, sourceMapReads: semaphore.NewWeighted(MaxSourceMapReads)}
}
