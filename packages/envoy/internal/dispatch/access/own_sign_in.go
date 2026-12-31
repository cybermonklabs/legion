package access

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"

// AtOwnSignIn is whether actor is a person at their own sign-in, as Resolve tells one from an
// agent. A rule that shows a caller a row because its person made it asks this: a person's agent
// is not shown what only its person may see.
func AtOwnSignIn(actor model.Actor) bool {
	return !readsAsAgent(actor)
}
