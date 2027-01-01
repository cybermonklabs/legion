package access

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/identity"
)

func TimeSignIn(signIn identity.Identity, r *http.Request) (string, error) {
	timed := core.AuthTimeOf(r.Context())
	timed.Start()
	defer timed.Stop()
	timed.Name(core.CredentialSignIn, signIn, r)
	return signIn.Login(r)
}
