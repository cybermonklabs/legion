//go:build alertcontrol

// The control build of the runner: the k-alerts check builds it with -tags alertcontrol and
// -ldflags "-X main.breakForControl=<break>", once with each break, and requires the assertion that
// break defeats to fail, so no assertion of that check passes on an instrument that cannot fail.
// No release build holds this file (release.go).

package main

import (
	"strconv"
	"time"
)

// breakForControl names the one rule this build gets wrong, one of the brokenX constants, or is
// empty for a control's build that names none.
var breakForControl string

// broken reports whether this build is a control's with the break name.
func broken(name string) bool { return breakForControl == name }

// processNonce names this process, for the forget-state control's dedupe keys alone.
var processNonce = strconv.FormatInt(time.Now().UnixNano(), 36)

// controlDedupeSuffix is what the forget-state control adds to each dedupe key: a key of this
// process alone, so the listener stores again what the runner before a restart sent.
func controlDedupeSuffix() string {
	if broken(brokenForgetState) {
		return "." + processNonce
	}
	return ""
}
