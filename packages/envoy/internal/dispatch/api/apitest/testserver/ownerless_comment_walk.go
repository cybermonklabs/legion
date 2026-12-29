//go:build testhooks

package testserver

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
)

func (request TourRequest) NamingRun(run string) TourRequest {
	header := request.Header.Clone()
	if header == nil {
		header = http.Header{}
	}
	header.Set(contracts.GoingRunHeader, run)
	request.Header = header
	return request
}
