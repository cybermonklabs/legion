package sightkit

import (
	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core/wirekit"
)

func PersonMentionRefusal(unknown *string) error {
	if unknown != nil {
		return wirekit.Errorf(apicode.MentionInput, "person %q has not signed in", *unknown)
	}
	return nil
}
