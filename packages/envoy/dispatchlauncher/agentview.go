package dispatchlauncher

import (
	"context"
	"crypto/rand"
	"fmt"

	"github.com/sjawhar/envoy/launcherwire"
)

// AgentView reads the launcher identity with one socket request.
// A nonempty detectedSession must agree with the launcher's session.
func AgentView(ctx context.Context, socket Socket, detectedSession string) (launcherwire.AgentIdentity, error) {
	answer, _, err := socket.exchange(ctx, launcherwire.AgentRequest{ID: rand.Text()})
	if err != nil {
		return launcherwire.AgentIdentity{}, err
	}
	identity := answer.(launcherwire.AgentIdentity)
	if identity.Session == "" || identity.Saved == "" {
		return launcherwire.AgentIdentity{}, &Error{Code: "LAUNCHER_MALFORMED_ANSWER", Detail: "The launcher answer requires a session and a saved directory."}
	}
	if detectedSession != "" && detectedSession != identity.Session {
		return launcherwire.AgentIdentity{}, &Error{
			Code:   "LAUNCHER_IDENTITY_CONFLICT",
			Detail: fmt.Sprintf("The launcher named session %q. Session detection found %q.", identity.Session, detectedSession),
		}
	}
	return identity, nil
}
