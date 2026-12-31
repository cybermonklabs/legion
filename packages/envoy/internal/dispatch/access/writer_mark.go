package access

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"

// WriterMark names the agent that a caller is among those of its person: by its session or by its personal token's id. A
// person at their own sign-in has none, and nor has the shared agent token, so an empty mark matches nobody.
func WriterMark(caller model.Actor) string {
	credential := caller.Credential
	switch {
	case credential == nil:
		return ""
	case credential.Session != "":
		return "session " + credential.Session
	case credential.TokenID != "":
		return "token " + credential.TokenID
	}
	return ""
}
