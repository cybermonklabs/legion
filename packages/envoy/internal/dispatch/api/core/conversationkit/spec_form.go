package conversationkit

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

// refuseSpecForm refuses, at its two call sites: the opening or hand-back of an approval request

// TermsUnheld reads the terms with no lock, so another approval can change them at once.
func TermsUnheld() core.TermsHold { return core.TermsHold{} }
