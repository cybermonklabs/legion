package core

import (
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func HoldsLink(word string) bool {
	return strings.Contains(word, "://")
}

func SessionOf(actor model.Actor) string {
	if actor.Kind == "session" {
		return actor.ID
	}
	return ""
}
