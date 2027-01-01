package core

import (
	"regexp"

	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

var CheckResultRequest = regexp.MustCompile(`^(step|delivery)/[A-Za-z0-9._:-]{1,128}$`)

func HoldsLink(word string) bool {
	return strings.Contains(word, "://")
}

func SessionOf(actor model.Actor) string {
	if actor.Kind == "session" {
		return actor.ID
	}
	return ""
}
