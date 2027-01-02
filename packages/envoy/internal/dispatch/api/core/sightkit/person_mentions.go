package sightkit

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
)

func PersonMentionRefusal(unknown *string) error {
	if unknown != nil {
		return wirekit.Errorf(apicode.MentionInput, "person %q has not signed in", *unknown)
	}
	return nil
}
