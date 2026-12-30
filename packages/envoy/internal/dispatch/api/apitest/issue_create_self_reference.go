//go:build testhooks

package apitest

import (
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func NamesReference(references []model.ChangedReference, kind, id string) bool {
	for _, reference := range references {
		if reference.Kind == kind && reference.ID == id {
			return true
		}
	}
	return false
}
