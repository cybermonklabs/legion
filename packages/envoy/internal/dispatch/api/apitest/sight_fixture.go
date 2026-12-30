//go:build testhooks

package apitest

import (
	"strings"
)

const (
	SightSeen       = "SEEN"
	SightHidden     = "HIDDEN"
	SightControl    = "control@example.com"
	SightOutsider   = "outsider@example.com"
	SightRestricted = "restricted@example.com"
)

const SightHiddenSession = "session-of-HIDDEN-0001"

const SightHandoffPhase = "plan"

func SightSpecOnly(pattern string) bool {
	return strings.HasSuffix(pattern, "/spec-form") || strings.HasSuffix(pattern, "/reviews")
}

func SightPrefix(id string) string {
	if len(id) < 8 {
		return id
	}
	return id[:8]
}
