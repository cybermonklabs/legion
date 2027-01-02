package access

import (
	"net/http"

	"github.com/cybermonklabs/legion/dispatch/internal/api/core"

	"github.com/cybermonklabs/legion/dispatch/internal/identity"
)

func TimeSignIn(signIn identity.Identity, r *http.Request) (string, error) {
	timed := core.AuthTimeOf(r.Context())
	timed.Start()
	defer timed.Stop()
	timed.Name(core.CredentialSignIn, signIn, r)
	return signIn.Login(r)
}
