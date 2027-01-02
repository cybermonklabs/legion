//go:build testhooks

package testserver

import (
	"maps"
)

func (request TourRequest) WithID(id string) TourRequest {
	path := maps.Clone(request.Path)
	path["id"] = id
	request.Path = path
	return request
}
