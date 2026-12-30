package rawapi

import "github.com/sjawhar/envoy/internal/cipher/oauthwire"

type CanonicalFieldLeak struct{ SessionUse *oauthwire.NumberedUse }

type SessionCredential struct {
	SessionUse *oauthwire.TokenUse
	Other      *oauthwire.NumberedUse
}
